/* Copyright © 2020 VMware, Inc. All Rights Reserved.
   SPDX-License-Identifier: Apache-2.0 */

package configmap

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"reflect"
	"strconv"
	"time"

	"dario.cat/mergo"
	configv1 "github.com/openshift/api/config/v1"
	"github.com/pkg/errors"
	operatorv1 "github.com/vmware/nsx-container-plugin-operator/pkg/apis/operator/v1"
	"github.com/vmware/nsx-container-plugin-operator/pkg/controller/sharedinfo"
	"github.com/vmware/nsx-container-plugin-operator/pkg/controller/statusmanager"
	"github.com/vmware/nsx-container-plugin-operator/pkg/nondisruptcert"
	operatortypes "github.com/vmware/nsx-container-plugin-operator/pkg/types"
	k8sutil "github.com/vmware/nsx-container-plugin-operator/pkg/util/k8s"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller"
	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	logf "sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/manager"
	"sigs.k8s.io/controller-runtime/pkg/predicate"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
	"sigs.k8s.io/controller-runtime/pkg/source"
)

var log = logf.Log.WithName("controller_configmap")

var appliedConfigMap *corev1.ConfigMap

// Add creates a new ConfigMap Controller and adds it to the Manager. The Manager will set fields on the Controller
// and Start it when the Manager is Started.
func Add(mgr manager.Manager, status *statusmanager.StatusManager, sharedInfo *sharedinfo.SharedInfo) error {
	return add(mgr, sharedInfo, newReconciler(mgr, status, sharedInfo))
}

// newReconciler returns a new reconcile.Reconciler
func newReconciler(mgr manager.Manager, status *statusmanager.StatusManager, sharedInfo *sharedinfo.SharedInfo) reconcile.Reconciler {
	configv1.Install(mgr.GetScheme())
	reconcileConfigMap := ReconcileConfigMap{
		client:     mgr.GetClient(),
		reader:     mgr.GetAPIReader(),
		scheme:     mgr.GetScheme(),
		status:     status,
		sharedInfo: sharedInfo,
	}

	log.Info(fmt.Sprintf("Reconciler get sharedInfo.AdaptorName %s", sharedInfo.AdaptorName))

	if sharedInfo.AdaptorName == "openshift4" {
		reconcileConfigMap.Adaptor = &ConfigMapOc{}
	} else {
		reconcileConfigMap.Adaptor = &ConfigMapK8s{}
	}
	return &reconcileConfigMap
}

// Create a Predicate with filter function used by Controllers to filter Events before they are provided to EventHandlers.
// Only event objects matching the watchNameSpace will be selected, otherwise filtered out.
func byNameSpaceFilter[T client.Object](watchNameSpace string) predicate.TypedPredicate[T] {
	return predicate.TypedFuncs[T]{
		CreateFunc: func(e event.TypedCreateEvent[T]) bool {
			return e.Object.GetNamespace() == watchNameSpace
		},
		DeleteFunc: func(e event.TypedDeleteEvent[T]) bool {
			return e.Object.GetNamespace() == watchNameSpace
		},
		UpdateFunc: func(e event.TypedUpdateEvent[T]) bool {
			return e.ObjectNew.GetNamespace() == watchNameSpace
		},
		GenericFunc: func(e event.TypedGenericEvent[T]) bool {
			return e.Object.GetNamespace() == watchNameSpace
		},
	}
}

// add adds a new Controller to mgr with r as the reconcile.Reconciler
func add(mgr manager.Manager, sharedInfo *sharedinfo.SharedInfo, r reconcile.Reconciler) error {
	// Create a new controller
	c, err := controller.New("configmap-controller", mgr, controller.Options{Reconciler: r})
	if err != nil {
		return err
	}

	reconcileConfigMap, ok := r.(*ReconcileConfigMap)
	if !ok {
		log.Info("Reconciler Interface to ReconcileConfigMap failed")
		return nil
	}

	watchedNamespace := reconcileConfigMap.status.OperatorNamespace
	if watchedNamespace == "" {
		// For NcpInstall, ConfigMap and Secret, we only want to watch a single namespace
		// Pass watchedNamespace into controller Watch func to filer out unexpected namespace changes.
		watchedNamespace = operatortypes.OperatorNamespace
	}
	// Watch for changes to primary resource NcpInstall CRD
	// The NcpInstall CRD changes may appear in mutiple namespaces, only changes from watched namespace of operator will be queued for handler
	// err = c.Watch(source.Kind(mgr.GetCache(),&operatorv1.NcpInstall{}, &handler.EnqueueRequestForObject{}))
	err = c.Watch(source.Kind(mgr.GetCache(), &operatorv1.NcpInstall{}, &handler.TypedEnqueueRequestForObject[*operatorv1.NcpInstall]{}, byNameSpaceFilter[*operatorv1.NcpInstall](watchedNamespace)))
	if err != nil {
		return err
	}

	// Watch for changes to primary resource ConfigMap
	// The configmap resource changes may appear in mutiple namespaces, only changes from watched namespace of operator will be queued for handler
	err = c.Watch(source.Kind(mgr.GetCache(), &corev1.ConfigMap{}, &handler.TypedEnqueueRequestForObject[*corev1.ConfigMap]{}, byNameSpaceFilter[*corev1.ConfigMap](watchedNamespace)))
	if err != nil {
		return err
	}

	if sharedInfo.AdaptorName == "openshift4" {
		// Watch for changes to primary resource Network CRD
		err = c.Watch(source.Kind(mgr.GetCache(), &configv1.Network{}, &handler.TypedEnqueueRequestForObject[*configv1.Network]{}))
		if err != nil {
			return err
		}
	} else {
		log.Info("Skipping watching Network CRD for non-Openshift4")
	}

	// Watch for changes to primary resource Secret
	// The Secret resouce changes may appear in mutiple namespaces, only changes from watched namespace of operator will be queued for handler
	err = c.Watch(source.Kind(mgr.GetCache(), &corev1.Secret{}, &handler.TypedEnqueueRequestForObject[*corev1.Secret]{}, byNameSpaceFilter[*corev1.Secret](watchedNamespace)))
	if err != nil {
		return err
	}

	// Watch for changes to primary resource ClusterRole
	err = c.Watch(source.Kind(mgr.GetCache(), &rbacv1.ClusterRole{}, &handler.TypedEnqueueRequestForObject[*rbacv1.ClusterRole]{}))
	if err != nil {
		return err
	}

	return nil
}

// blank assignment to verify that ReconcileConfigMap implements reconcile.Reconciler
var _ reconcile.Reconciler = &ReconcileConfigMap{}

// ReconcileConfigMap reconciles a ConfigMap object
type ReconcileConfigMap struct {
	// This client, initialized using mgr.Client() above, is a split client
	// that reads objects from the cache and writes to the apiserver
	client     client.Client
	reader     client.Reader
	scheme     *runtime.Scheme
	status     *statusmanager.StatusManager
	sharedInfo *sharedinfo.SharedInfo
	Adaptor
}

func (r *ReconcileConfigMap) Validate(configmap *corev1.ConfigMap, spec *configv1.NetworkSpec) error {
	errs := []error{}

	errs = append(errs, r.validateConfigMap(configmap)...)
	errs = append(errs, r.validateClusterNetwork(spec)...)

	if len(errs) > 0 {
		return errors.Errorf("invalid configuration: %q", errs)
	}
	return nil
}

// Reconcile reads that state of the cluster for a ConfigMap object and makes changes based on the state read
// and what is in the ConfigMap.Spec
// Note:
// The Controller will requeue the Request to be processed again if the returned error is non-nil or
// Result.Requeue is true, otherwise upon completion it will remove the work from the queue.
func (r *ReconcileConfigMap) Reconcile(ctx context.Context, request reconcile.Request) (reconcile.Result, error) {
	reqLogger := log.WithValues("Request.Namespace", request.Namespace, "Request.Name", request.Name)
	watchedNamespace := r.status.OperatorNamespace
	if watchedNamespace == "" {
		log.Info(fmt.Sprintf("ConfigMapController can only watch a single namespace, defaulting to: %s",
			operatortypes.OperatorNamespace))
		watchedNamespace = operatortypes.OperatorNamespace
	}

	if request.Namespace == watchedNamespace {
		if request.Name == operatortypes.ConfigMapName {
			reqLogger.Info("Reconciling nsx-ncp-operator ConfigMap change")
			if wake := r.sharedInfo.RequestNDCProbe; wake != nil {
				wake()
			}
		} else if request.Name == operatortypes.NcpInstallCRDName {
			reqLogger.Info("Reconciling ncp-install CRD change")
		} else if request.Name == operatortypes.NsxSecret {
			reqLogger.Info("Reconciling nsx-secret change")
			if wake := r.sharedInfo.RequestNDCProbe; wake != nil {
				wake()
			}
		} else if request.Name == operatortypes.LbSecret {
			reqLogger.Info("Reconciling lb-secret change")
		} else {
			reqLogger.Info("Received unsupported change")
			return reconcile.Result{}, nil
		}
	} else if request.Namespace == "" && request.Name == operatortypes.NetworkCRDName {
		reqLogger.Info("Reconciling cluster Network CRD change")
	} else if request.Namespace == "" && request.Name == operatortypes.OperatorRoleName {
		// The operator's ClusterRole/ClusterRoleBinding/ServiceAccount have the same name "nsx-ncp-operator",
		// we only watch the ClusterRole.
		reqLogger.Info("Reconciling nsx-ncp-operator ClusterRole change")
	} else {
		log.V(4).Info(fmt.Sprintf("Received change from unexpected namespace: %s", request.Namespace))
		return reconcile.Result{}, nil
	}

	// Fetch ncp-install CRD instance
	ncpInstallCrd := &operatorv1.NcpInstall{}
	err := r.client.Get(context.TODO(), types.NamespacedName{
		Name:      operatortypes.NcpInstallCRDName,
		Namespace: watchedNamespace,
	}, ncpInstallCrd)
	if err != nil {
		if apierrors.IsNotFound(err) {
			log.Info(fmt.Sprintf("%s CRD is not found", operatortypes.NcpInstallCRDName))
			r.status.SetDegraded(statusmanager.OperatorConfig, "NoNcpInstallCRD",
				fmt.Sprintf("%s CRD is not found", operatortypes.NcpInstallCRDName))
			return reconcile.Result{}, nil
		}
		// Error reading the object - requeue the request.
		r.status.SetDegraded(statusmanager.OperatorConfig, "InvalidNcpInstallCRD",
			fmt.Sprintf("Failed to get operator CRD: %v", err))
		return reconcile.Result{Requeue: true}, err
	}
	ncpReplicas := ncpInstallCrd.Spec.NcpReplicas
	if ncpReplicas == 0 {
		// still log the event for troubleshooting purposes
		log.Info("NcpReplicas was set to 0 and NCP won't be operational!")
	}

	addNodeTag := ncpInstallCrd.Spec.AddNodeTag
	if addNodeTag != r.sharedInfo.AddNodeTag {
		log.Info(fmt.Sprintf("addNodeTag is changing from %v to %v", r.sharedInfo.AddNodeTag, addNodeTag))
		if addNodeTag == false {
			cachedNodeSet := map[string](*statusmanager.NodeStatus){}
			r.status.SetFromNodes(cachedNodeSet)
		}
		r.sharedInfo.AddNodeTag = addNodeTag
	}

	ncpNodeSelector := ncpInstallCrd.Spec.NsxNcpSpec.NodeSelector
	ncpTolerations := ncpInstallCrd.Spec.NsxNcpSpec.Tolerations
	nsxNodeAgentDsTolerations := ncpInstallCrd.Spec.NsxNodeAgentDsSpec.Tolerations

	// Fetch the ConfigMap instance
	instance := &corev1.ConfigMap{}
	instanceName := types.NamespacedName{
		Namespace: watchedNamespace,
		Name:      operatortypes.ConfigMapName,
	}
	err = r.client.Get(context.TODO(), instanceName, instance)
	if err != nil {
		if apierrors.IsNotFound(err) {
			// Request object not found, could have been deleted after reconcile request.
			// Owned objects are automatically garbage collected. For additional cleanup logic use finalizers.
			// Return and don't requeue
			log.Info(fmt.Sprintf("%s ConfigMap is not found", operatortypes.ConfigMapName))
			r.status.SetDegraded(statusmanager.OperatorConfig, "NoOperatorConfig",
				fmt.Sprintf("%s ConfigMap is not found", operatortypes.ConfigMapName))
			return reconcile.Result{}, nil
		}
		// Error reading the object - requeue the request.
		r.status.SetDegraded(statusmanager.OperatorConfig, "InvalidOperatorConfig",
			fmt.Sprintf("Failed to get operator ConfigMap: %v", err))
		return reconcile.Result{Requeue: true}, err
	}

	// Get network CRD configuration
	networkConfig, err := r.getNetworkConfig(r)
	if err != nil {
		if apierrors.IsNotFound(err) {
			// Request object not found, could have been deleted after reconcile request.
			// Owned objects are automatically garbage collected. For additional cleanup logic use finalizers.
			// Return and don't requeue
			log.Info("Cluster network CRD is not found")
			r.status.SetDegraded(statusmanager.ClusterConfig, "NoClusterConfig", "Cluster network CRD is not found")
			return reconcile.Result{}, nil
		}
		r.status.SetDegraded(statusmanager.ClusterConfig, "InvalidClusterConfig",
			fmt.Sprintf("Failed to get cluster network CRD: %v", err))
		return reconcile.Result{Requeue: true}, err
	}

	// Fill default configurations
	if err = r.FillDefaults(instance, &networkConfig.Spec); err != nil {
		r.status.SetDegraded(statusmanager.OperatorConfig, "FillDefaultsError",
			fmt.Sprintf("Failed to fill default configurations: %v", err))
		return reconcile.Result{}, err
	}

	// Validate configurations
	if err = r.Validate(instance, &networkConfig.Spec); err != nil {
		r.status.SetDegraded(statusmanager.OperatorConfig, "InvalidOperatorConfig",
			fmt.Sprintf("The operator configuration is invalid: %v", err))
		return reconcile.Result{}, err
	}

	// Get nsx-secret and lb-secret
	opNsxSecret := &corev1.Secret{}
	err = r.reader.Get(ctx, types.NamespacedName{Namespace: watchedNamespace, Name: operatortypes.NsxSecret}, opNsxSecret)
	if err != nil {
		if !apierrors.IsNotFound(err) {
			log.Error(err, "Failed to get operator nsx-secret")
			return reconcile.Result{}, err
		}
		opNsxSecret = nil
	}
	if opNsxSecret != nil {
		err = FillNsxAuthCfg(instance, opNsxSecret)
		if err != nil {
			return reconcile.Result{}, err
		}
	} else {
		log.Info(fmt.Sprintf("%s is not set", operatortypes.NsxSecret))
	}

	opLbSecret := &corev1.Secret{}
	err = r.client.Get(context.TODO(), types.NamespacedName{Namespace: watchedNamespace, Name: operatortypes.LbSecret}, opLbSecret)
	if err != nil {
		if !apierrors.IsNotFound(err) {
			log.Error(err, "Failed to get operator lb-secret")
			return reconcile.Result{}, err
		}
		opLbSecret = nil
	}
	if opLbSecret != nil {
		err = FillLbCertCfg(instance, opLbSecret)
		if err != nil {
			return reconcile.Result{}, err
		}
	} else {
		log.Info(fmt.Sprintf("%s is not set", operatortypes.LbSecret))
	}

	ndcEnabled, liveReload := false, false
	rolloutGeneration := ""
	if r.sharedInfo.AdaptorName == "openshift4" {
		var reloadRejected bool
		ndcEnabled, liveReload, reloadRejected, err = configureTrustReload(instance, opNsxSecret)
		if err != nil {
			return reconcile.Result{}, err
		}
		if reloadRejected {
			log.Info("Forced NDC reload rejected for uncertified NCP image; using rollout")
		}
		if ndcEnabled && opNsxSecret == nil {
			// A source deletion requires administrative recovery. Leave the
			// last downstream generation in place until a new source exists.
			r.status.SetDegraded(statusmanager.OperatorConfig, "NDCSourceMissing",
				fmt.Sprintf("ndc_enabled is true but Secret %s/%s is missing. Restore tls.ca and the NSX credentials to resume configuration updates.",
					watchedNamespace, operatortypes.NsxSecret))
			return reconcile.Result{}, nil
		}
		if ndcEnabled && !liveReload && len(opNsxSecret.Data[nondisruptcert.TrustKey]) > 0 {
			rolloutGeneration = nondisruptcert.TrustDigest(opNsxSecret.Data[nondisruptcert.TrustKey])
		}
	}

	// Render configurations
	objs, err := Render(instance, &ncpReplicas, &ncpNodeSelector, &ncpTolerations, &nsxNodeAgentDsTolerations,
		opNsxSecret, opLbSecret)
	if err != nil {
		log.Error(err, "Failed to render configurations")
		r.status.SetDegraded(statusmanager.OperatorConfig, "RenderConfigError",
			fmt.Sprintf("Failed to render operator configuration: %v", err))
		return reconcile.Result{}, err
	}

	// Update shared info
	r.updateSharedInfoWithNsxNcpResources(objs)
	r.sharedInfo.NetworkConfig = networkConfig

	// Generate applied operator ConfigMap
	if appliedConfigMap == nil {
		ncpConfigMap := &corev1.ConfigMap{}
		err = r.client.Get(context.TODO(), types.NamespacedName{Namespace: operatortypes.NsxNamespace, Name: operatortypes.NcpConfigMapName}, ncpConfigMap)
		if err != nil {
			if !apierrors.IsNotFound(err) {
				log.Error(err, "Failed to get nsx-ncp ConfigMap")
			}
			ncpConfigMap = nil
		}
		agentConfigMap := &corev1.ConfigMap{}
		err = r.client.Get(context.TODO(), types.NamespacedName{Namespace: operatortypes.NsxNamespace, Name: operatortypes.NodeAgentConfigMapName}, agentConfigMap)
		if err != nil {
			if !apierrors.IsNotFound(err) {
				log.Error(err, "Failed to get nsx-node-agent ConfigMap")
			}
			agentConfigMap = nil
		}
		if ncpConfigMap != nil && agentConfigMap != nil {
			appliedConfigMap = &corev1.ConfigMap{}
			appliedConfigMap.Data = make(map[string]string)
			err = GenerateOperatorConfigMap(appliedConfigMap, ncpConfigMap, agentConfigMap)
			if err != nil {
				r.status.SetDegraded(statusmanager.OperatorConfig, "InternalError",
					fmt.Sprintf("Failed to generate operator ConfigMap: %v", err))
				return reconcile.Result{}, err
			}
		}
	}

	// Compare with previous configurations
	networkConfigChanged := true
	if r.sharedInfo.NetworkConfig != nil {
		networkConfigChanged = r.HasNetworkConfigChange(networkConfig, r.sharedInfo.NetworkConfig)
		if !networkConfigChanged {
			networkConfigChanged = IsMTUChanged(instance, appliedConfigMap)
		}
	}
	needChange, err := NeedApplyChange(instance, appliedConfigMap)
	if err != nil {
		return reconcile.Result{}, err
	}
	trustOnlyUpdate := false
	if !needChange.ncp {
		var trustOnly bool
		trustOnly, needChange.ncp, err = r.secretChanges(opNsxSecret, opLbSecret)
		if err != nil {
			return reconcile.Result{}, err
		}
		trustOnlyUpdate = trustOnly && liveReload
		if trustOnly && !liveReload && rolloutGeneration == "" {
			needChange.ncp = true
		}
	}

	// Check if nsx-node-agent and nsx-ncp-bootstrap DaemonSet changed
	nsxNodeAgentDsChanged := false
	nsxNodeAgentDsChanged, err = r.isNsxNodeAgentDsChanged(&nsxNodeAgentDsTolerations)
	if err != nil {
		log.Error(err, "Failed to get nsxNodeAgentDsChanged")
		return reconcile.Result{Requeue: true}, err
	}

	if !nsxNodeAgentDsChanged {
		log.Info("no new nsx-node-agent and nsx-ncp-bootstrap DaemonSet need to apply")
	} else {
		log.Info("nsx-node-agent and nsx-ncp-bootstrap DaemonSet changed")
	}

	var ncpDeployment *appsv1.Deployment
	if !needChange.ncp && !needChange.agent && !needChange.bootstrap {
		// Check for absent DaemonSets, then compare the live NCP Deployment.
		anyMonitoredResDeleted, err := r.isAnyMonitoredDaemonSetDeleted()
		if err != nil {
			return reconcile.Result{Requeue: true}, err
		} else if !anyMonitoredResDeleted {
			var ncpDeploymentChanged bool
			ncpDeploymentChanged, ncpDeployment, err = r.isNcpDeploymentChanged(ncpReplicas, &ncpNodeSelector, &ncpTolerations, rolloutGeneration)
			if err != nil {
				return reconcile.Result{Requeue: true}, err
			}

			if !ncpDeploymentChanged {
				log.Info("no new nsx-ncp deployment needs to apply")
			} else {
				log.Info("nsx-ncp deployment changed")
			}

			if !ncpDeploymentChanged && !nsxNodeAgentDsChanged {
				if trustOnlyUpdate {
					// Apply only the downstream Secret for a trust-only live reload.
					objs, err = trustSecretObjects(objs)
					if err != nil {
						r.status.SetDegraded(statusmanager.OperatorConfig, "RenderConfigError", err.Error())
						return reconcile.Result{}, err
					}
				} else {
					if networkConfigChanged {
						err = updateNetworkStatus(ctx, networkConfig, instance, r)
						if err != nil {
							r.status.SetDegraded(statusmanager.ClusterConfig, "UpdateNetworkStatusError",
								fmt.Sprintf("Failed to update network status: %v", err))
							return reconcile.Result{}, err
						}
					}
					r.status.SetNotDegraded(statusmanager.ClusterConfig)
					r.status.SetNotDegraded(statusmanager.OperatorConfig)
					return reconcile.Result{}, nil
				}
			}
		}
	}

	// Apply objects to K8s cluster
	for _, obj := range objs {
		if len(obj.GetName()) == 0 {
			continue
		}
		// Mark the object to be GC'd if the owner is deleted
		err = r.setControllerReference(r, networkConfig, obj)
		if err != nil {
			err = errors.Wrapf(err, "could not set reference for (%s) %s/%s", obj.GroupVersionKind(), obj.GetNamespace(), obj.GetName())
			r.status.SetDegraded(statusmanager.OperatorConfig, "ApplyObjectsError",
				fmt.Sprintf("Failed to apply objects: %v", err))
			return reconcile.Result{}, err
		}

		name := obj.GetName()
		namespace := obj.GetNamespace()
		if name == operatortypes.NsxNcpDeploymentName && namespace == operatortypes.NsxNamespace {
			if rolloutGeneration != "" {
				if err := unstructured.SetNestedField(obj.Object, rolloutGeneration, "spec", "template", "metadata", "annotations", ndcRolloutAnnotation); err != nil {
					return reconcile.Result{}, err
				}
			}
			if !needChange.ncp {
				// Retain our previously applied rollout annotation when SSA
				// reconciles an unrelated object or a new trust generation.
				current := ncpDeployment
				if current == nil {
					current = &appsv1.Deployment{}
					if err := r.client.Get(ctx, types.NamespacedName{Namespace: namespace, Name: name}, current); err != nil && !apierrors.IsNotFound(err) {
						return reconcile.Result{}, err
					}
				}
				if existing := current.Spec.Template.Annotations["updateTimeStamp"]; existing != "" {
					if err := unstructured.SetNestedField(obj.Object, existing, "spec", "template", "metadata", "annotations", "updateTimeStamp"); err != nil {
						return reconcile.Result{}, err
					}
				}
			}
		}
		// Redeploy NCP pods with patching NCP Deployment for detecting configmap sections impacting on NCP
		// NCP_IMAGE or nsx-ncp replicas changes could be handled in ApplyObject with rendered Deployment obj
		if appliedConfigMap != nil && needChange.ncp {
			if name == operatortypes.NsxNcpDeploymentName && namespace == operatortypes.NsxNamespace {
				if err = patchObjSpecAnnotations(obj, operatortypes.NsxNcpDeploymentName); err != nil {
					r.status.SetDegraded(statusmanager.OperatorConfig, "patchDeploySpecError",
						fmt.Sprintf("Deployment %s is not using the latest configuration updates because: %v",
							operatortypes.NsxNcpDeploymentName, err))
					return reconcile.Result{}, err
				}
			}
		}
		// Redeploy nsx-node-agent pods when detecting configmap sections impacting on nsx-node-agent
		if appliedConfigMap != nil && needChange.agent {
			if name == operatortypes.NsxNodeAgentDsName && namespace == operatortypes.NsxNamespace {
				if err = patchObjSpecAnnotations(obj, operatortypes.NsxNodeAgentDsName); err != nil {
					r.status.SetDegraded(statusmanager.OperatorConfig, "patchDaemonSetSpecError",
						fmt.Sprintf("DaemonSet %s is not using the latest configuration updates because: %v",
							operatortypes.NsxNodeAgentDsName, err))
					return reconcile.Result{}, err
				}
			}
		}
		// Redeploy nsx-ncp-bootstrap pods when detecting configmap sections impacting on nsx-ncp-bootstrap
		if appliedConfigMap != nil && needChange.bootstrap {
			if name == operatortypes.NsxNcpBootstrapDsName && namespace == operatortypes.NsxNamespace {
				if err = patchObjSpecAnnotations(obj, operatortypes.NsxNcpBootstrapDsName); err != nil {
					r.status.SetDegraded(statusmanager.OperatorConfig, "patchDaemonSetSpecError",
						fmt.Sprintf("DaemonSet %s is not using the latest configuration updates because: %v",
							operatortypes.NsxNcpBootstrapDsName, err))
					return reconcile.Result{}, err
				}
			}
		}

		// Since PodSecurityPolicy is not supported any longer starting k8s >= v1.25.0,
		// So, it's good that using runtime k8s version decides to apply PodSecurityPolicy or not
		if obj.GroupVersionKind().Kind == "PodSecurityPolicy" {
			if !r.sharedInfo.PodSecurityPolicySupport {
				log.V(1).Info("PodSecurityPolicy is not supported from k8s >= v1.25.0")
				continue
			}
		}
		if err = r.client.Apply(ctx, client.ApplyConfigurationFromUnstructured(obj), client.FieldOwner("nsx-ncp-operator"), client.ForceOwnership); err != nil {
			log.Error(err, fmt.Sprintf("could not apply (%s) %s/%s", obj.GroupVersionKind(), obj.GetNamespace(), obj.GetName()))
			r.status.SetDegraded(statusmanager.OperatorConfig, "ApplyOperatorConfig",
				fmt.Sprintf("Failed to apply operator configuration: %v", err))
			return reconcile.Result{}, err
		}
	}

	appliedConfigMap = instance

	// Update network CRD status
	if networkConfigChanged {
		err = updateNetworkStatus(ctx, networkConfig, instance, r)
		if err != nil {
			r.status.SetDegraded(statusmanager.ClusterConfig, "UpdateNetworkStatusError",
				fmt.Sprintf("Failed to update network status: %v", err))
			return reconcile.Result{}, err
		}
	}

	r.status.SetNotDegraded(statusmanager.ClusterConfig)
	r.status.SetNotDegraded(statusmanager.OperatorConfig)
	return reconcile.Result{}, nil
}

func updateNetworkStatus(ctx context.Context, networkConfig *configv1.Network, configMap *corev1.ConfigMap, r *ReconcileConfigMap) error {
	status := buildNetworkStatus(networkConfig, configMap)
	// Render information
	networkConfig.Status = status
	data, err := k8sutil.ToUnstructured(networkConfig)
	if err != nil {
		log.Error(err, "Failed to render configurations")
		return err
	}

	if data != nil {
		data.SetManagedFields(nil)
		data.SetResourceVersion("")
		data.SetUID("")
		// Remove 'spec' field from the apply configuration so that the operator
		// only applies status/metadata changes, avoiding schema validation
		// failures on uninitialized 'spec.networkDiagnostics' fields.
		unstructured.RemoveNestedField(data.Object, "spec")
		if err := r.client.Apply(ctx, client.ApplyConfigurationFromUnstructured(data), client.FieldOwner("nsx-ncp-operator"), client.ForceOwnership); err != nil {
			log.Error(err, fmt.Sprintf("Could not apply (%s) %s/%s", data.GroupVersionKind(),
				data.GetNamespace(), data.GetName()))
			return err
		}
	} else {
		log.Error(err, "Retrieved data for updating network status is empty.")
		return err
	}
	log.Info("Successfully updated Network Status")
	return nil
}

func buildNetworkStatus(networkConfig *configv1.Network, configMap *corev1.ConfigMap) configv1.NetworkStatus {
	// Values extracted from spec are serviceNetwork and clusterNetworkCIDR.
	// HostPrefix is ignored.
	status := configv1.NetworkStatus{}
	for _, snet := range networkConfig.Spec.ServiceNetwork {
		status.ServiceNetwork = append(status.ServiceNetwork, snet)
	}

	for _, cnet := range networkConfig.Spec.ClusterNetwork {
		status.ClusterNetwork = append(status.ClusterNetwork,
			configv1.ClusterNetworkEntry{
				CIDR: cnet.CIDR,
			})
	}
	status.NetworkType = networkConfig.Spec.NetworkType
	// Set MTU
	mtu := getOptionInConfigMap(configMap, "nsx_node_agent", "mtu")
	status.ClusterNetworkMTU, _ = strconv.Atoi(mtu)
	return status
}

func deleteExistingPods(c client.Client, component string) error {
	var period int64 = 5
	policy := metav1.DeletePropagationForeground
	label := map[string]string{"component": component}
	err := c.DeleteAllOf(context.TODO(), &corev1.Pod{}, client.InNamespace(operatortypes.NsxNamespace),
		client.MatchingLabels(label), client.PropagationPolicy(policy), client.GracePeriodSeconds(period))
	if err != nil {
		log.Error(err, fmt.Sprintf("Failed to delete pod %s", component))
		return err
	}
	log.Info(fmt.Sprintf("Successfully deleted pod %s", component))
	return nil
}

// Patch deployment or Ds: "spec:template" field to trigger k8s to redeploy pods with
// updated spec using a rolling update strategy, which is default setting.
func patchObjSpecAnnotations(obj *unstructured.Unstructured, component string) error {
	template, found, err := unstructured.NestedMap(obj.Object, "spec", "template")
	if err != nil || !found || template == nil {
		log.Error(err, fmt.Sprintf("Object template not found or error in spec: %s", component))
		if err == nil && !found {
			err = errors.New("Object template not found")
		}
		return err
	}

	timeStamp := time.Now().Format(time.RFC3339)
	annotations := map[string]interface{}{
		"metadata": map[string]interface{}{
			"annotations": map[string]interface{}{
				"updateTimeStamp": timeStamp,
			},
		},
	}

	if err = mergo.Merge(&template, annotations); err != nil {
		log.Error(err, fmt.Sprintf("Merge Object: %s annotations failed", component))
		return err
	}

	// patch annotations
	if err = unstructured.SetNestedField(obj.Object, template, "spec", "template"); err != nil {
		log.Error(err, fmt.Sprintf("Patch Object: %s Spec Template annotations failed", component))
		return err
	} else {
		log.Info(fmt.Sprintf("Patch Object: %s Spec Template annotations were successful", component))
		return nil
	}
}

func (r *ReconcileConfigMap) updateSharedInfoWithNsxNcpResources(objs []*unstructured.Unstructured) {
	for _, obj := range objs {
		if obj.GetName() == operatortypes.NsxNodeAgentDsName {
			r.sharedInfo.NsxNodeAgentDsSpec = obj.DeepCopy()
		} else if obj.GetName() == operatortypes.NsxNcpBootstrapDsName {
			r.sharedInfo.NsxNcpBootstrapDsSpec = obj.DeepCopy()
		} else if obj.GetName() == operatortypes.NsxNcpDeploymentName {
			r.sharedInfo.NsxNcpDeploymentSpec = obj.DeepCopy()
		}
	}
	log.Info("Updated shared info with Nsx Ncp Resources")
}

func (r *ReconcileConfigMap) isAnyMonitoredDaemonSetDeleted() (bool, error) {
	monitoredResNames := []string{
		operatortypes.NsxNodeAgentDsName,
		operatortypes.NsxNcpBootstrapDsName,
	}
	for _, monitoredResName := range monitoredResNames {
		resExists, err := operatortypes.CheckIfNCPK8sResourceExists(
			r.client, monitoredResName)
		if err != nil {
			return false, err
		} else if !resExists {
			log.Info(fmt.Sprintf(
				"Monitored resource %s not found", monitoredResName))
			return true, nil
		}
	}
	return false, nil
}

const ndcRolloutAnnotation = "nsx.vmware.com/ndc-rollout-generation"

func (r *ReconcileConfigMap) isNcpDeploymentChanged(ncpReplicas int32,
	ncpNodeSelector *map[string]string, ncpTolerations *[]corev1.Toleration, rolloutGeneration string,
) (bool, *appsv1.Deployment, error) {
	ncpDeployment := &appsv1.Deployment{}
	err := r.client.Get(context.TODO(), types.NamespacedName{Namespace: operatortypes.NsxNamespace, Name: operatortypes.NsxNcpDeploymentName},
		ncpDeployment)
	if err != nil {
		if apierrors.IsNotFound(err) {
			return true, ncpDeployment, nil
		}
		return false, nil, err
	}
	if ncpDeployment.Spec.Template.Annotations[ndcRolloutAnnotation] != rolloutGeneration {
		return true, ncpDeployment, nil
	}
	prevImage := ncpDeployment.Spec.Template.Spec.Containers[0].Image
	currImage := os.Getenv(operatortypes.NcpImageEnv)

	prevNodeSelector := ncpDeployment.Spec.Template.Spec.NodeSelector
	isNodeSelectorEqual := reflect.DeepEqual(&prevNodeSelector, ncpNodeSelector)
	if isNodeSelectorEqual == false {
		log.Info(fmt.Sprintf("NCP NodeSelector is changed to %v", *ncpNodeSelector))
	}

	prevTolerations := ncpDeployment.Spec.Template.Spec.Tolerations
	isTolerationsEqual := reflect.DeepEqual(&prevTolerations, ncpTolerations)
	if isTolerationsEqual == false {
		log.Info(fmt.Sprintf("NCP Tolerations is changed to %v", *ncpTolerations))
	}

	if prevImage != currImage || ncpReplicas != *ncpDeployment.Spec.Replicas ||
		!isNodeSelectorEqual || !isTolerationsEqual {
		return true, ncpDeployment, nil
	}
	return false, ncpDeployment, nil
}

func (r *ReconcileConfigMap) isNsxNodeAgentDsChanged(nsxNodeAgentDsTolerations *[]corev1.Toleration) (bool, error) {
	nsxNodeAgentDs := &appsv1.DaemonSet{}
	err := r.client.Get(context.TODO(), types.NamespacedName{Namespace: operatortypes.NsxNamespace, Name: operatortypes.NsxNodeAgentDsName},
		nsxNodeAgentDs)
	if err != nil {
		if apierrors.IsNotFound(err) {
			return true, nil
		}
		return false, err
	}

	prevTolerations := nsxNodeAgentDs.Spec.Template.Spec.Tolerations
	isTolerationsEqual := reflect.DeepEqual(prevTolerations, *nsxNodeAgentDsTolerations)
	if isTolerationsEqual == false {
		log.Info(fmt.Sprintf("Nsx Node Agent DaemonSet Tolerations is changed to %v", *nsxNodeAgentDsTolerations))
	}

	if !isTolerationsEqual {
		return true, nil
	}
	return false, nil
}

func (r *ReconcileConfigMap) secretChanges(opNsxSecret, opLbSecret *corev1.Secret) (trustOnly, rollout bool, err error) {
	downstream := &corev1.Secret{}
	if err := r.client.Get(context.TODO(), types.NamespacedName{Namespace: operatortypes.NsxNamespace, Name: operatortypes.NsxSecret}, downstream); err != nil && !apierrors.IsNotFound(err) {
		return false, true, err
	}
	if opNsxSecret == nil {
		opNsxSecret = &corev1.Secret{}
	}
	if compareKey(opNsxSecret, downstream, "tls.crt") || compareKey(opNsxSecret, downstream, "tls.key") {
		return false, true, nil
	}
	caChanged := compareKey(opNsxSecret, downstream, nondisruptcert.TrustKey)
	lb := &corev1.Secret{}
	if err := r.client.Get(context.TODO(), types.NamespacedName{Namespace: operatortypes.NsxNamespace, Name: operatortypes.LbSecret}, lb); err != nil && !apierrors.IsNotFound(err) {
		return false, true, err
	}
	if secretNotEqual(opLbSecret, lb) {
		return false, true, nil
	}
	return caChanged, false, nil
}

func compareKey(s1 *corev1.Secret, s2 *corev1.Secret, key string) bool {
	// This function returns true if the values for key in the two secrets s1 and s2 differ
	// Consider missing keys as empty entries
	s1Value := s1.Data[key]
	s2Value := s2.Data[key]
	if s1Value == nil {
		s1Value = []byte{}
	}
	if s2Value == nil {
		s2Value = []byte{}
	}
	return bytes.Compare(s1Value, s2Value) != 0
}

func secretNotEqual(s1 *corev1.Secret, s2 *corev1.Secret) bool {
	if s1 == nil {
		s1 = &corev1.Secret{}
	}
	if s2 == nil {
		s2 = &corev1.Secret{}
	}
	return compareKey(s1, s2, "tls.crt") || compareKey(s1, s2, "tls.key") || compareKey(s1, s2, nondisruptcert.TrustKey)
}

// trustSecretObjects narrows a live trust-only update to the operand Secret.
func trustSecretObjects(objs []*unstructured.Unstructured) ([]*unstructured.Unstructured, error) {
	for _, obj := range objs {
		if obj.GetKind() == "Secret" && obj.GetName() == operatortypes.NsxSecret && obj.GetNamespace() == operatortypes.NsxNamespace {
			return []*unstructured.Unstructured{obj}, nil
		}
	}
	return nil, fmt.Errorf("rendered manifests lack trust Secret %s/%s", operatortypes.NsxNamespace, operatortypes.NsxSecret)
}
